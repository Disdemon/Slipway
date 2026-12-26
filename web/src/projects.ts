import type { Project, Service } from './api'
import { setPrefs, usePrefs } from './prefs'

// How someone keeps their projects (ADR-098): pinned ones first, then in the
// order they picked, each with a color if they like.
export type ProjectOrder = 'name' | 'changed' | 'own'
export type ProjectPrefs = { sort?: ProjectOrder; order?: string[]; pinned?: string[]; colors?: Record<string, string> }

export function inOrder(projects: Project[], services: Service[], p: ProjectPrefs = {}): Project[] {
  const pinned = new Set(p.pinned)
  const changed = (x: Project) => services.reduce((last, s) => (s.project === x.name && s.updated_at > last ? s.updated_at : last), '')
  const at = new Map((p.order ?? []).map((n, i) => [n, i]))
  // They arrive by name. Those made since the last drag come last.
  const by = {
    name: () => 0,
    changed: (a: Project, b: Project) => changed(b).localeCompare(changed(a)),
    own: (a: Project, b: Project) => (at.get(a.name) ?? Infinity) - (at.get(b.name) ?? Infinity) || a.name.localeCompare(b.name),
  }[p.sort ?? 'name']
  return [...projects].sort((a, b) => Number(pinned.has(b.name)) - Number(pinned.has(a.name)) || by(a, b))
}

export const useProjectPrefs = () => usePrefs().projects ?? {}
export const setProjects = (now: ProjectPrefs, change: ProjectPrefs) => setPrefs({ projects: { ...now, ...change } })
