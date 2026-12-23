import type { HeldView, Service, SharedVariables } from './api'

// Changes that wait to be reviewed (ADR-065). The dashboard's forms show and
// edit a service as it will be; everything else shows it as it runs.

export function staged(s: Service): Service {
  if (!s.held) return s
  return { ...s, spec: s.held.spec, secret_keys: s.held.secret_keys, build_vars: s.held.build_vars as Service['build_vars'] }
}

export function stagedShared(v: SharedVariables): SharedVariables {
  return v.held ? { ...v, env: v.held.spec.env ?? {}, secret_keys: v.held.secret_keys } : v
}

// saveText is what a button that saves a setting says: with changes
// reviewed, saving deploys nothing yet.
export const saveText = (s: { review_changes?: boolean }) => (s.review_changes ? 'Save' : 'Save and deploy')

export const savedText = (s: { review_changes?: boolean }) => (s.review_changes ? 'Saved, not deployed yet' : 'Saved')

// leftOut says that a redeploy of what runs now does not take along what waits.
export function leftOut(s: Service): string {
  const n = s.held?.changes.length ?? 0
  return n === 0 ? '' : n === 1 ? ' The change that is not deployed yet keeps waiting.' : ` The ${n} changes that are not deployed yet keep waiting.`
}

// waits reports whether one change of a service waits.
export const waits = (s: { held?: HeldView }, id: string) => !!s.held?.changes.some((c) => c.id === id)

