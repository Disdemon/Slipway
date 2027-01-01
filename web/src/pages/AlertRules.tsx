import { useState, type FormEvent } from 'react'
import { api, type AlertRule, type AlertRulePatch } from '../api'
import { useResource } from '../live'
import { useCan } from '../me'
import { Button, Card, ErrorNote, Field, Input, Modal, Pill } from '../ui'

// The built-in alert rules (ADR-054): switched on or off, and their
// thresholds and durations, for everyone or for one project. A project
// inherits what everyone has until it changes something.

// RulesCard shows everyone's rules, or, with a project, the ones that
// project can tune. Admins change everyone's; Developers a project's.
export function RulesCard({ project, title = 'Rules' }: { project?: string; title?: string }) {
  const rules = useResource(['alert-rules', project ?? ''], () => api.alertRules(project))
  const admin = useCan('admin')
  const developer = useCan('developer')
  const editable = project ? developer : admin
  const [editing, setEditing] = useState<AlertRule | null>(null)
  const [error, setError] = useState('')
  const level = project ? 'project' : 'global'

  const run = async (change: () => Promise<unknown>) => {
    setError('')
    try {
      await change()
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    }
    rules.reload()
  }

  return (
    <Card title={title}>
      <p className="border-b border-line px-5 py-3 text-xs text-zinc-500">
        {project
          ? 'This project uses the rules on the Alerts page. Here you can change a limit or turn a rule off for this project only.'
          : 'These apply to every project. A project can change a threshold or duration, or switch a rule off, in its own settings.'}
      </p>
      {(error || rules.error) && <div className="px-5 py-4"><ErrorNote>{error || rules.error}</ErrorNote></div>}
      <ul className="divide-y divide-line">
        {(rules.data ?? []).map((r) => {
          const changed = [r.enabled_from, r.threshold_from, r.for_from].includes(level)
          // Off for everyone stays off for a project.
          const locked = !!project && !r.enabled && r.enabled_from === 'global'
          return (
            <li key={r.id} className="flex items-start gap-4 px-5 py-3">
              <div className="min-w-0 flex-1">
                <div className="flex flex-wrap items-center gap-2 text-sm font-medium text-zinc-100">
                  {r.name}
                  {!r.enabled && <Pill>{r.enabled_from === 'global' && project ? 'off for everyone' : 'off'}</Pill>}
                </div>
                <div className="text-xs text-zinc-500">{r.description}</div>
                {(r.threshold !== undefined || r.for_seconds !== undefined) && (
                  <div className="mt-1 flex flex-wrap gap-x-3 text-xs text-zinc-400">
                    {r.threshold !== undefined && <Value label="Threshold" value={thresholdText(r)} from={r.threshold_from} />}
                    {r.for_seconds !== undefined && <Value label={durationLabel(r)} value={durationText(r.for_seconds)} from={r.for_from} />}
                  </div>
                )}
              </div>
              {editable && (
                <>
                  {changed && (
                    <Button size="sm" variant="ghost" aria-label={`Reset ${r.name}`} title={project ? 'Inherit again' : 'Back to the built-in values'}
                      onClick={() => run(() => api.resetAlertRule(r.id, project))}>Reset</Button>
                  )}
                  {(r.threshold !== undefined || r.for_seconds !== undefined) && (
                    <Button size="sm" variant="ghost" aria-label={`Edit ${r.name}`} onClick={() => setEditing(r)}>Edit</Button>
                  )}
                </>
              )}
              <Switch checked={r.enabled} label={r.name} disabled={!editable || locked}
                onChange={(on) => run(() => api.setAlertRule(r.id, { enabled: on }, project))} />
            </li>
          )
        })}
      </ul>
      {editing && (
        <RuleDialog rule={editing} project={project} onClose={() => setEditing(null)}
          onSaved={() => { setEditing(null); rules.reload() }} />
      )}
    </Card>
  )
}

const sources = { default: 'default', global: 'set for everyone', project: 'set for this project' }

function Value({ label, value, from }: { label: string; value: string; from?: AlertRule['threshold_from'] }) {
  return (
    <span>
      <span className="text-zinc-500">{label}</span> {value}
      {from && <span className="text-zinc-500"> ({sources[from]})</span>}
    </span>
  )
}

function durationLabel(r: AlertRule) {
  return r.id === 'restart_loop' ? 'Within' : r.id === 'error_rate' ? 'Over' : 'For'
}

function thresholdText(r: AlertRule) {
  return r.unit === 'percent' ? `${r.threshold}%` : `${r.threshold} ${r.unit}`
}

// durationText writes seconds as the dialog reads them: 0, 90s, 5m, 1h30m.
function durationText(seconds: number) {
  if (seconds === 0) return '0'
  const h = Math.floor(seconds / 3600)
  const m = Math.floor((seconds % 3600) / 60)
  const s = seconds % 60
  return `${h ? `${h}h` : ''}${m ? `${m}m` : ''}${s ? `${s}s` : ''}`
}

// parseDuration reads 0, 90s, 5m or 1h30m as seconds, or null if it is none.
function parseDuration(text: string): number | null {
  if (text === '0') return 0
  const match = /^(?:(\d+)h)?(?:(\d+)m)?(?:(\d+)s)?$/.exec(text)
  if (!text || !match) return null
  return Number(match[1] ?? 0) * 3600 + Number(match[2] ?? 0) * 60 + Number(match[3] ?? 0)
}

function RuleDialog({ rule, project, onClose, onSaved }: {
  rule: AlertRule
  project?: string
  onClose: () => void
  onSaved: () => void
}) {
  const level = project ? 'project' : 'global'
  const inherit = project ? 'Leave empty to use what everyone has.' : 'Leave empty for the built-in value.'
  // A field holds only what was set here; the placeholder shows what is in
  // effect.
  const [threshold, setThreshold] = useState(rule.threshold_from === level ? String(rule.threshold) : '')
  const [duration, setDuration] = useState(rule.for_from === level ? durationText(rule.for_seconds ?? 0) : '')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')

  const save = async (e: FormEvent) => {
    e.preventDefault()
    setError('')
    const patch: AlertRulePatch = {}
    if (rule.threshold !== undefined) patch.threshold = threshold === '' ? null : Number(threshold)
    if (rule.for_seconds !== undefined) {
      const seconds = duration.trim() === '' ? null : parseDuration(duration.trim())
      if (seconds === null && duration.trim() !== '') {
        setError('Write a duration as 90s, 5m, 1h or 0.')
        return
      }
      patch.for_seconds = seconds
    }
    setBusy(true)
    try {
      await api.setAlertRule(rule.id, patch, project)
      onSaved()
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
      setBusy(false)
    }
  }

  return (
    <Modal title={project ? `${rule.name} in ${project}` : rule.name} onClose={onClose}>
      <form onSubmit={save} className="space-y-4 text-sm">
        {rule.threshold !== undefined && (
          <Field label={`Threshold (${rule.unit})`} hint={inherit}>
            <Input inputMode="numeric" value={threshold} placeholder={String(rule.threshold)}
              onChange={(e) => setThreshold(e.target.value.replace(/\D/g, ''))} />
          </Field>
        )}
        {rule.for_seconds !== undefined && (
          <Field label={rule.id === 'restart_loop' ? 'Restarts are counted over' : rule.id === 'error_rate' ? 'Requests are counted over' : 'Only after it has held for'} hint={`Such as 90s, 5m or 1h. ${inherit}`}>
            <Input mono value={duration} placeholder={durationText(rule.for_seconds)} onChange={(e) => setDuration(e.target.value)} />
          </Field>
        )}
        {error && <ErrorNote>{error}</ErrorNote>}
        <div className="flex justify-end gap-2">
          <Button variant="ghost" onClick={onClose}>Cancel</Button>
          <Button type="submit" variant="accent" busy={busy}>Save</Button>
        </div>
      </form>
    </Modal>
  )
}

function Switch({ checked, label, disabled, onChange }: { checked: boolean; label: string; disabled?: boolean; onChange: (on: boolean) => void }) {
  return (
    <button type="button" role="switch" aria-checked={checked} aria-label={label} disabled={disabled} onClick={() => onChange(!checked)}
      className={`relative mt-0.5 h-5 w-9 shrink-0 rounded-full transition-colors disabled:cursor-not-allowed disabled:opacity-50 ${checked ? 'bg-accent' : 'bg-line-strong'}`}>
      <span className={`absolute left-0 top-0.5 size-4 rounded-full transition-transform ${checked ? 'translate-x-4.5 bg-accent-ink' : 'translate-x-0.5 bg-white'}`} />
    </button>
  )
}
