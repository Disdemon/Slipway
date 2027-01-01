import type { Service } from './api'

// Websites without a container (ADR-121): an app that is only files, which
// the edge proxy serves itself.

export const isSite = (s: Pick<Service, 'spec'>) => !!s.spec.site

// folderOf is the folder the website is in: the one somebody named, or the
// one its build found.
export const folderOf = (s: Service) => s.spec.site?.folder || foundIn(s)?.folder || ''

export const foundIn = (s: Service) => s.build.site ?? s.spec.site?.found ?? undefined

// needsContainer names what only a container can have.
export const needsContainer = (s: Service): string[] => [
  !!s.spec.volumes?.length && 'its folders that are kept', !!s.spec.files?.length && 'its config files', !!s.spec.ports?.length && 'its server ports',
  !!(s.spec.command?.length || s.spec.entrypoint?.length) && 'its start command', !!s.spec.pre_deploy && 'its pre-deploy command', !!s.autoscale && 'its automatic scaling', !!s.spec.trace && 'the following of its requests',
].filter((x): x is string => !!x)

// fallbackText says what a visitor gets at an address the website has no file for.
export function fallbackText(s: Service): string {
  const chosen = s.spec.site?.fallback
  if (chosen === 'index') return 'index.html'
  if (chosen === 'not_found') return '404.html'
  return foundIn(s)?.index ? 'index.html' : '404.html'
}

const KEY = 'dokforge.website.later'
const later = (): string[] => { try { return JSON.parse(localStorage.getItem(KEY) ?? '[]') as string[] } catch { return [] } }

// offered reports whether to suggest it: its build found only files, nothing
// it has needs a container, and nobody said not now.
export const offered = (s: Service) =>
  !!s.build.site && !s.spec.site && !s.database && !s.spec.once && !s.preview && !s.held?.spec.site && needsContainer(s).length === 0 && !later().includes(s.id)

export const notNow = (s: Service) => { try { localStorage.setItem(KEY, JSON.stringify([...later(), s.id].slice(-200))) } catch { /* it is only asked again */ } }
