import { api, type Service } from '../api'
import { leftOut } from '../held'
import { Confirm, toast } from '../ui'

// A website without a container has nothing to restart.
export const canRestart = (s: Service) => !!s.spec.image && !s.spec.site && !s.moves?.some((m) => !m.finished_at)

// Restart is a redeploy, under the name people look for.
export function Restart({ s, onClose }: { s: Service; onClose: () => void }) {
  // Two of these cannot run side by side (ADR-006).
  const offline = !!(s.spec.volumes?.length || s.spec.ports?.length)
  const once = !!s.spec.once
  return (
    <Confirm title={once ? `Run ${s.name} again?` : `Restart ${s.name}?`} confirm={once ? 'Run again' : 'Restart'}
      body={once ? <>It runs again from the start.{leftOut(s)}</>
        : <>It starts again with the same version. {offline ? 'It is offline for a moment, as only one copy can use its files or port.' : 'The current one keeps running until the new one is ready.'}{leftOut(s)}</>}
      onConfirm={async () => {
        await api.redeploy(s.project, s.environment, s.name)
        toast(once ? `Running ${s.name} again` : `Restarting ${s.name}`)
      }} onClose={onClose} />
  )
}
