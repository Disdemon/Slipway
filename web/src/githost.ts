// The pages of a commit on the site its repository is on.

type Kind = 'github' | 'gitlab' | 'gitea' | 'bitbucket'
export type GitPages = { commit: (sha: string) => string; compare: (from: string, to: string) => string }

const known: Record<string, Kind> = { 'github.com': 'github', 'gitlab.com': 'gitlab', 'bitbucket.org': 'bitbucket', 'codeberg.org': 'gitea' }

const place = (repository: string) => {
  try {
    const u = new URL(repository.trim().replace(/^git@([^:/]+):/, 'https://$1/'))
    return /^https?:$/.test(u.protocol) ? u : undefined
  } catch {
    return undefined
  }
}

// gitPages are nothing for a site that is neither well known nor connected:
// where it has its commits cannot be told from an address.
export function gitPages(repository: string, connected: { provider: Kind; base_url: string }[] = []): GitPages | undefined {
  const u = place(repository)
  if (!u) return undefined
  const kind = known[u.host.replace(/^www\./, '')] ?? connected.find((c) => place(c.base_url)?.host === u.host)?.provider
  const path = u.pathname.replace(/\/+$/, '').replace(/\.git$/, '')
  if (!kind || path.split('/').length < 3) return undefined
  // Without a name or password that is in the address.
  const at = `${u.protocol}//${u.host}${path}`
  return {
    github: { commit: (sha: string) => `${at}/commit/${sha}`, compare: (from: string, to: string) => `${at}/compare/${from}...${to}` },
    gitea: { commit: (sha: string) => `${at}/commit/${sha}`, compare: (from: string, to: string) => `${at}/compare/${from}...${to}` },
    gitlab: { commit: (sha: string) => `${at}/-/commit/${sha}`, compare: (from: string, to: string) => `${at}/-/compare/${from}...${to}` },
    bitbucket: { commit: (sha: string) => `${at}/commits/${sha}`, compare: (from: string, to: string) => `${at}/branches/compare/${to}..${from}` },
  }[kind]
}

// wellKnown says that no connection is needed to know the site.
export const wellKnown = (repository: string) => !!gitPages(repository)
