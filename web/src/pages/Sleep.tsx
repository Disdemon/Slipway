import { useState } from 'react'
import { api, type Service } from '../api'
import { asleep, minutesText } from '../diagnose'
import { Button, ErrorNote, Status, Time, toast } from '../ui'

// sleepChoices are the times offered, with the one already set.
export const sleepChoices = (now = 0) =>
  [...new Set([5, 15, 30, 60, 240, 1440, now])].filter(Boolean).sort((a, b) => a - b)

const seconds = (ms: number) => (ms < 950 ? 'under a second' : ms < 1500 ? '1 second' : `${Math.round(ms / 1000)} seconds`)

// WakeButton starts a sleeping service now, for whoever does not want the
// next visitor to wait.
export function WakeButton({ s, onWoken, onError }: { s: Service; onWoken: () => void; onError: (text: string) => void }) {
  const [busy, setBusy] = useState(false)
  return (
    <Button size="sm" busy={busy} onClick={async () => {
      setBusy(true)
      onError('')
      try {
        await api.wake(s.project, s.environment, s.name)
        toast(`${s.name} is awake`)
      } catch (e) {
        onError(e instanceof Error ? e.message : String(e))
      }
      setBusy(false)
      onWoken()
    }}>{busy ? 'Waking' : 'Wake now'}</Button>
  )
}

// SleepCard sets when a service sleeps (ADR-070).
export function SleepCard({ s, canEdit, onChanged }: { s: Service; canEdit: boolean; onChanged: () => void }) {
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const after = s.sleep_after_minutes ?? 0
  const sleep = s.status?.sleep
  const save = async (minutes: number) => {
    setBusy(true)
    setError('')
    try {
      await api.setSleep(s.project, s.environment, s.name, minutes)
      toast(minutes ? `${s.name} sleeps after ${minutesText(minutes)} without visitors` : `${s.name} stays awake`)
      onChanged()
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    }
    setBusy(false)
  }
  return (
    <section aria-label="Sleep when idle" className="rounded-xl border border-line">
      <header className="flex flex-wrap items-center justify-between gap-3 px-4 py-3">
        <div className="min-w-0">
          <h3 className="text-sm font-medium text-zinc-200">Sleep when nobody visits</h3>
          <div className="mt-0.5 text-xs">
            {after > 0 && s.cannot_sleep ? <Status tone="warn">Stays awake: {s.cannot_sleep}</Status>
              : asleep(s) ? <Status tone="idle">Asleep{sleep?.asleep_since && <>, stopped <Time iso={sleep.asleep_since} /></>}</Status>
              : s.cannot_sleep ? <Status tone="idle">Not available for this app</Status>
              : after > 0 ? <Status tone="ok">On: awake now</Status>
              : <Status tone="idle">Off: always awake</Status>}
          </div>
        </div>
        <div className="flex items-center gap-2">
          <select aria-label="Sleep after" value={after} disabled={!canEdit || busy || (!after && !!s.cannot_sleep)} onChange={(e) => void save(Number(e.target.value))}
            className="h-8 rounded-lg border border-line bg-canvas px-2 text-xs text-zinc-200 focus:border-accent focus:outline-none disabled:opacity-60">
            <option value={0}>Never</option>
            {sleepChoices(after).map((n) => <option key={n} value={n}>After {minutesText(n)}</option>)}
          </select>
        </div>
      </header>
      <div className="space-y-2 border-t border-line px-4 py-3 text-xs text-zinc-400">
        {!after && s.cannot_sleep ? <p>It cannot sleep: {s.cannot_sleep}.</p> : (
          <>
            <p>
              While asleep it uses no memory or CPU. Its files are kept, but what it held only in memory is lost, such as
              some apps' logins. The next visitor wakes it and waits while it starts.
              {!!sleep?.wake_ms && <> The last wake, <Time iso={sleep.woken_at} />, took {seconds(sleep.wake_ms)}.</>}
            </p>
            <p>
              Any request to its domains keeps it awake or wakes it, also from search engines and outside monitoring
              services. DokForge's own uptime checks do not. Do not use this for an app that does work when nobody is
              visiting, such as sending emails on a timer, or one that your other services call.
            </p>
          </>
        )}
        {error && <ErrorNote>{error}</ErrorNote>}
      </div>
    </section>
  )
}
