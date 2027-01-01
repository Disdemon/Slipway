import { useState, type ReactNode } from 'react'
import { api, can, type Device, type User, type Want } from '../api'
import { apple, install, installed, support, turnOff, turnOn, useInstall, useMine } from '../device'
import { useResource } from '../live'
import { Link } from '../router'
import { Button, Card, Confirm, ErrorNote, Icon, Loading, Pill, Switch, Time, toast, type IconName } from '../ui'

// The member's own devices: this one, and the others that get notifications
// (docs/adr/0115-on-your-phone.md).

const errText = (e: unknown) => (e instanceof Error ? e.message : String(e))

const kinds: { id: Want; label: string; about: string; for: 'viewer' | 'developer' | 'admin' }[] = [
  { id: 'alerts', label: 'Alerts', about: 'An app stops, a deploy fails, a disk fills up. You also get a silent update when it is over.', for: 'viewer' },
  { id: 'approvals', label: 'Fixes to approve', about: 'The AI proposed a fix that waits for someone’s approval.', for: 'developer' },
  { id: 'updates', label: 'New versions', about: 'A newer DokForge is ready to install.', for: 'admin' },
]

function Wants({ user, value, onChange, disabled }: { user: User; value: Want[]; onChange: (w: Want[]) => void; disabled?: boolean }) {
  const ai = useResource(['ai-settings'], api.aiSettings).data
  return (
    <div role="group" aria-label="What to notify you about" className="divide-y divide-line rounded-lg border border-line">
      {kinds.filter((k) => can(user, k.for)).map((k) => (
        <label key={k.id} className="flex cursor-pointer items-center gap-4 px-3.5 py-2.5">
          <span className="min-w-0 flex-1">
            <span className="block text-sm text-zinc-100">{k.label}</span>
            <span className="block text-xs text-zinc-400">{k.about}{k.id === 'approvals' && ai?.configured === false && ' The AI is not set up here yet, so there are none.'}</span>
          </span>
          <Switch checked={value.includes(k.id)} disabled={disabled} onChange={(e) => onChange(e.target.checked ? [...value, k.id] : value.filter((w) => w !== k.id))} />
        </label>
      ))}
    </div>
  )
}

function Part({ icon, title, side, children }: { icon: IconName; title: string; side?: ReactNode; children: ReactNode }) {
  return (
    <div className="flex gap-3.5 px-5 py-4">
      <Icon name={icon} className="mt-0.5 size-[18px] shrink-0 text-zinc-400" />
      <div className="min-w-0 flex-1 space-y-3">
        <div className="flex min-h-7 flex-wrap items-center justify-between gap-2">
          <h3 className="text-sm font-medium text-zinc-100">{title}</h3>
          {side}
        </div>
        {children}
      </div>
    </div>
  )
}

function AddToHomeScreen() {
  return (
    <ol className="list-decimal space-y-1 pl-5 text-sm text-zinc-300 marker:text-zinc-500">
      <li>In Safari, tap <b className="font-medium text-zinc-100">Share</b>, the square with an arrow pointing up. It may be under <b className="font-medium text-zinc-100">•••</b>.</li>
      <li>Choose <b className="font-medium text-zinc-100">Add to Home Screen</b>.</li>
      <li>Open DokForge from there, sign in, and go to <b className="font-medium text-zinc-100">Menu → Settings → Your devices</b>.</li>
    </ol>
  )
}

function InstallPart() {
  const offer = useInstall()
  if (installed()) {
    return <Part icon="phone" title="Installed" side={<Pill tone="ok">Done</Pill>}><p className="text-sm text-zinc-400">DokForge is an app on this device, in a window of its own.</p></Part>
  }
  return (
    <Part icon="phone" title="Install DokForge" side={offer && <Button size="sm" variant="accent" onClick={() => void install()}>Install</Button>}>
      <p className="text-sm text-zinc-400">
        It then opens from its own icon, without the browser around it.
        {!offer && !apple && ' Look in your browser’s menu for Install, Add to Home screen or, in Safari on a Mac, Add to Dock.'}
      </p>
      {apple && <AddToHomeScreen />}
    </Part>
  )
}

function NotifyPart({ user, device, onChange }: { user: User; device?: Device; onChange: () => void }) {
  const key = useResource(['device-key'], api.deviceKey)
  const all = kinds.filter((k) => can(user, k.for)).map((k) => k.id)
  const [busy, setBusy] = useState('')
  const [error, setError] = useState('')
  const run = async (what: string, f: () => Promise<unknown>) => {
    setBusy(what)
    setError('')
    try {
      await f()
      onChange()
    } catch (e) {
      setError(errText(e))
    } finally {
      setBusy('')
    }
  }
  const can_ = support()
  const title = 'Notifications'
  if (can_ !== 'yes') {
    return (
      <Part icon="bell" title={title}>
        <p className="text-sm text-zinc-400">
          {can_ === 'https' && 'Browsers allow notifications only at an address that starts with https. Open DokForge at its https address instead of this one.'}
          {can_ === 'home-screen' && 'An iPhone or iPad allows them once DokForge is on its Home Screen. Follow the steps above first.'}
          {can_ === 'no' && (apple ? 'They need iOS 16.4 or later. Update it in the settings of your device.' : 'This browser cannot show notifications from a website. Try another, or your phone.')}
        </p>
      </Part>
    )
  }
  if (!device) {
    return (
      <Part icon="bell" title={title} side={<Pill>Off</Pill>}>
        <p className="text-sm text-zinc-400">Know when an app stops, a deploy fails{can(user, 'developer') && ' or a fix waits for your approval'}, even while DokForge is closed. Once they are on, you choose what they are about.</p>
        {Notification.permission === 'denied'
          ? <p className="text-sm text-amber-300">This browser blocks notifications from DokForge. Allow them in its settings for this site, then reload the page.</p>
          : <Button variant="accent" busy={busy === 'on'} className="max-sm:h-10 max-sm:w-full"
            onClick={() => void run('on', () => (key.data ? turnOn(user.id, key.data.key, all) : Promise.reject(new Error(key.error ?? 'Not ready yet. Try again in a moment.')))
              .then(() => toast('Notifications are on')))}>Turn on notifications</Button>}
        {error && <ErrorNote>{error}</ErrorNote>}
        <p className="text-xs text-zinc-500">They travel through your browser maker’s service, such as Google’s or Apple’s, encrypted so that only this device can read them.</p>
      </Part>
    )
  }
  return (
    <Part icon="bell" title={title} side={<Pill tone="ok">On</Pill>}>
      <Wants user={user} value={device.wants} disabled={!!busy} onChange={(w) => void run('wants', () => (w.length ? api.setDeviceWants(device.id, w) : turnOff(device.id)))} />
      {device.error && <p className="text-sm text-amber-300">The last one did not arrive: {device.error}.</p>}
      {error && <ErrorNote>{error}</ErrorNote>}
      <div className="flex flex-wrap gap-2">
        <Button size="sm" busy={busy === 'test'} disabled={!!busy} onClick={() => void run('test', () => api.testDevice(device.id).then(() => toast('Sent. It should be here in a moment.')))}>Send a test</Button>
        <Button size="sm" variant="ghost" busy={busy === 'off'} disabled={!!busy} onClick={() => void run('off', () => turnOff(device.id))}>Turn off</Button>
      </div>
    </Part>
  )
}

export function DevicesCards({ user }: { user: User }) {
  const res = useResource(['devices'], api.devices)
  const here = useMine(user.id)
  const [remove, setRemove] = useState<Device | null>(null)
  const list = res.data ?? []
  const others = list.filter((d) => d.id !== here)
  return (
    <>
      <Card title="This device">
        <div className="divide-y divide-line">
          <InstallPart />
          {res.data ? <NotifyPart user={user} device={list.find((d) => d.id === here)} onChange={res.reload} /> : res.error ? <div className="p-5"><ErrorNote>{res.error}</ErrorNote></div> : <Loading />}
        </div>
      </Card>
      {others.length > 0 && (
        <Card title="Your other devices">
          <p className="border-b border-line px-5 py-3 text-sm text-zinc-400">
            Removing one only stops its notifications. Lost it? <Link to="/settings#account" className="text-zinc-200 underline underline-offset-2">Change your password</Link>: that signs it out, but also removes your API tokens, disconnects your AI tools and stops notifications everywhere.
          </p>
          <ul className="divide-y divide-line text-sm">
            {others.map((d) => (
              <li key={d.id} className="flex items-center gap-3 px-5 py-3">
                <Icon name={/iPhone|iPad|Android/.test(d.name) ? 'phone' : 'monitor'} className="size-4 shrink-0 text-zinc-500" />
                <span className="min-w-0 flex-1">
                  <span className="block truncate font-medium text-zinc-100">{d.name}</span>
                  <span className="block text-xs text-zinc-400">
                    {d.gone ? <span className="text-amber-300">Stopped taking notifications. Open DokForge there to start them again.</span>
                      : <>{kinds.filter((k) => d.wants.includes(k.id)).map((k) => k.label).join(', ')} · {d.sent_at ? <>last notified <Time iso={d.sent_at} /></> : 'nothing sent yet'}</>}
                  </span>
                </span>
                <Button size="sm" variant="ghost" aria-label={`Remove ${d.name}`} onClick={() => setRemove(d)}>Remove</Button>
              </li>
            ))}
          </ul>
        </Card>
      )}
      {remove && (
        <Confirm title={`Remove ${remove.name}?`} confirm="Remove" danger
          body="It gets no more notifications, but stays signed in. To sign it out too, change your password, which also removes your API tokens and disconnects your AI tools."
          onConfirm={async () => { await api.removeDevice(remove.id); res.reload() }}
          onClose={() => setRemove(null)} />
      )}
    </>
  )
}
