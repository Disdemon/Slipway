import { useEffect, useMemo, useRef, useState } from 'react'
import { api, type GitConnection, type GitHubInfo, type GitHubInstallation, type GitHubRepository } from '../api'
import { useResource } from '../live'
import { Link, navigate } from '../router'
import { Button, Card, Confirm, CopyButton, ErrorNote, Icon, Input, Pill, Time } from '../ui'

// The GitHub App: one per DokForge, made from a manifest on GitHub's own
// page, then installed on the accounts whose repositories it builds. See
// docs/adr/0011-github-app.md.

// Codes GitHub sent back that were already handled: React runs effects
// twice in development, and a code works once.
const handled = new Set<string>()

// useGitHubReturn finishes what GitHub sent the browser back to
// /settings/github with: a new app's code, or an installation.
function useGitHubReturn(onDone: (note: string) => void, onError: (err: string) => void) {
  useEffect(() => {
    if (window.location.pathname !== '/settings/github') return
    const q = new URLSearchParams(window.location.search)
    const code = q.get('code')
    const state = q.get('state')
    const installation = Number(q.get('installation_id'))
    const key = code ?? (installation ? `i${installation}` : '')
    navigate('/settings#git', { replace: true, keepScroll: true })
    if (!key || handled.has(key)) return
    handled.add(key)
    const work = code
      ? api.githubConnect(code, state ?? '').then((info) => {
          onDone(`${info.app?.name ?? 'The app'} is ready. Install it on the accounts whose repositories DokForge builds.`)
          // Straight on to installing it, as GitHub's own flow would.
          if (info.install_url && (info.installations ?? []).length === 0) window.location.assign(info.install_url)
        })
      : installation
        ? api.githubInstalled(installation).then((info) => {
            const inst = info.installations.find((i) => i.id === installation)
            onDone(inst ? `Installed on ${inst.account}.` : 'Installed.')
          })
        : Promise.resolve()
    work.catch((e: unknown) => onError(e instanceof Error ? e.message : String(e)))
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])
}

export function GitHubCard() {
  const gh = useResource(['github'], api.github)
  const [note, setNote] = useState('')
  const [error, setError] = useState('')
  const [disconnect, setDisconnect] = useState(false)
  useGitHubReturn(
    (n) => { setNote(n); gh.reload() },
    (e) => setError(e),
  )
  const info = gh.data

  return (
    <Card
      title={<span className="flex items-center gap-2"><Icon name="git" className="size-4 text-zinc-400" />GitHub</span>}
      actions={info?.connected && <Pill tone="ok">Connected</Pill>}
    >
      <div className="space-y-4 px-5 py-4">
        {error && <ErrorNote>{error}</ErrorNote>}
        {note && <div className="rounded-lg border border-emerald-500/25 bg-emerald-500/10 px-3 py-2 text-sm text-emerald-200">{note}</div>}
        {gh.error && <ErrorNote>{gh.error}</ErrorNote>}
        {info && (info.connected ? <Connected info={info} onDisconnect={() => setDisconnect(true)} /> : <Connect info={info} onError={setError} />)}
      </div>
      {disconnect && info?.app && (
        <Confirm
          title={`Disconnect ${info.app.name}?`}
          body={
            <>
              DokForge forgets the app: pushes and pull requests stop arriving through it, and private repositories it
              reached can no longer be built. The app stays on GitHub; delete it there at{' '}
              <a href={info.app.html_url} target="_blank" rel="noreferrer" className="text-accent-strong underline underline-offset-2">{info.app.html_url}</a>.
            </>
          }
          confirm="Disconnect"
          danger
          onConfirm={async () => {
            await api.githubDisconnect()
            setNote('')
            gh.reload()
          }}
          onClose={() => setDisconnect(false)}
        />
      )}
    </Card>
  )
}

function Connect({ info, onError }: { info: GitHubInfo; onError: (e: string) => void }) {
  const [owner, setOwner] = useState<'me' | 'org'>('me')
  const [org, setOrg] = useState('')
  const [writes, setWrites] = useState(false)
  const [busy, setBusy] = useState(false)

  // GitHub makes the app from a manifest posted by the browser, then sends
  // it back with a code.
  const create = async () => {
    setBusy(true)
    onError('')
    try {
      const form = await api.githubManifest(window.location.origin, owner === 'org' ? org.trim() : '', writes)
      const f = document.createElement('form')
      f.method = 'post'
      f.action = form.url
      const field = document.createElement('input')
      field.type = 'hidden'
      field.name = 'manifest'
      field.value = form.manifest
      f.appendChild(field)
      document.body.appendChild(f)
      f.submit()
      // If the browser stays, such as on coming back from GitHub, the
      // button works again.
      setTimeout(() => setBusy(false), 8000)
    } catch (e) {
      onError(e instanceof Error ? e.message : String(e))
      setBusy(false)
    }
  }

  return (
    <div className="space-y-4">
      <p className="text-sm leading-relaxed text-zinc-400">
        Connect GitHub once and pick repositories when you create a service. Pushes and pull requests arrive on their own,
        private repositories build, and each commit and pull request shows its build and deployment. DokForge creates a
        GitHub App that belongs to you; nothing goes through a third party.
      </p>
      <ul className="grid gap-1.5 text-xs text-zinc-500 sm:grid-cols-2">
        <li className="flex items-center gap-2"><Icon name="check" className="size-3.5 text-emerald-400" />{writes ? 'Writes code only in fixes you approve' : 'Reads code, never writes it'}</li>
        <li className="flex items-center gap-2"><Icon name="check" className="size-3.5 text-emerald-400" />Commit statuses and deployments</li>
        <li className="flex items-center gap-2"><Icon name="check" className="size-3.5 text-emerald-400" />One comment per pull request preview</li>
        <li className="flex items-center gap-2"><Icon name="check" className="size-3.5 text-emerald-400" />Checks fork authors before previews</li>
      </ul>
      {info.blocked ? (
        <div className="rounded-lg border border-amber-500/25 bg-amber-500/10 px-3 py-2.5 text-sm text-amber-200">{info.blocked}.</div>
      ) : (
        <div className="space-y-3 rounded-lg border border-line bg-canvas/60 p-3">
          <div className="flex flex-wrap items-center gap-4 text-sm">
            <span className="text-xs font-medium text-zinc-400">Owner</span>
            <label className="flex items-center gap-2"><input type="radio" checked={owner === 'me'} onChange={() => setOwner('me')} className="accent-accent" />My GitHub account</label>
            <label className="flex items-center gap-2"><input type="radio" checked={owner === 'org'} onChange={() => setOwner('org')} className="accent-accent" />An organization</label>
            {owner === 'org' && <Input mono value={org} onChange={(e) => setOrg(e.target.value)} placeholder="acme" aria-label="Organization" className="w-44" />}
          </div>
          <label className="flex items-start gap-2 text-sm">
            <input type="checkbox" checked={writes} onChange={(e) => setWrites(e.target.checked)} className="mt-0.5 accent-accent" />
            <span>Let DokForge open pull requests
              <span className="block text-xs text-zinc-500">For fixes of your code that the AI writes and someone approves. This lets the app push branches to your repositories. You can allow it later on GitHub instead.</span>
            </span>
          </label>
          <div className="flex items-center justify-between gap-3">
            <span className="text-xs text-zinc-500">GitHub asks you to confirm, then sends you back here to install it.</span>
            <Button variant="accent" busy={busy} disabled={owner === 'org' && !org.trim()} onClick={create}>
              <Icon name="git" /> Create GitHub App
            </Button>
          </div>
        </div>
      )}
    </div>
  )
}

// settingsURL is where an installation's repositories are chosen on GitHub.
const settingsURL = (i: GitHubInstallation) =>
  i.account_type === 'Organization'
    ? `https://github.com/organizations/${encodeURIComponent(i.account)}/settings/installations/${i.id}`
    : `https://github.com/settings/installations/${i.id}`

function Connected({ info, onDisconnect }: { info: GitHubInfo; onDisconnect: () => void }) {
  const app = info.app!
  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-2.5">
        <div className="min-w-0">
          <a href={app.html_url} target="_blank" rel="noreferrer" className="inline-flex items-center gap-1.5 font-medium text-zinc-100 hover:underline">
            {app.name}<Icon name="external" className="size-3.5 text-zinc-500" />
          </a>
          <div className="text-xs text-zinc-500">Owned by {app.owner} · made <Time iso={app.created_at} /></div>
        </div>
        <a href={info.install_url} className="inline-flex h-8 shrink-0 items-center gap-1.5 rounded-lg border border-line bg-raised px-3 text-sm text-zinc-200 hover:bg-hover">
          <Icon name="plus" /> Install on an account
        </a>
      </div>
      {info.installations.length === 0 ? (
        <div className="rounded-lg border border-amber-500/25 bg-amber-500/10 px-3 py-2.5 text-sm text-amber-200">
          Not installed anywhere yet: install it on the accounts whose repositories DokForge should build.
        </div>
      ) : (
        <ul className="divide-y divide-line rounded-lg border border-line">
          {info.installations.map((i) => (
            <li key={i.id} className="flex items-center justify-between gap-3 px-3 py-2.5 text-sm">
              <div className="flex min-w-0 items-center gap-2.5">
                <span className="grid size-7 place-items-center rounded-md bg-raised text-xs font-semibold uppercase text-zinc-300">{i.account.slice(0, 1)}</span>
                <div className="min-w-0">
                  <div className="truncate text-zinc-100">{i.account}</div>
                  <div className="text-xs text-zinc-500">{i.repository_selection === 'selected' ? 'Selected repositories' : 'All repositories'} · {i.account_type.toLowerCase()}</div>
                </div>
                {i.suspended && <Pill tone="warn">Suspended</Pill>}
              </div>
              <a href={settingsURL(i)} target="_blank" rel="noreferrer" className="shrink-0 text-xs text-zinc-400 hover:text-zinc-100">Choose repositories</a>
            </li>
          ))}
        </ul>
      )}
      {info.webhook_url && (
        <div className="flex items-center gap-2 text-xs text-zinc-500">
          Events arrive at <span className="truncate font-mono text-zinc-400">{info.webhook_url}</span>
          <CopyButton text={info.webhook_url} />
        </div>
      )}
      <div className="flex justify-end border-t border-line pt-3">
        <Button variant="ghost" size="sm" onClick={onDisconnect}>Disconnect</Button>
      </div>
    </div>
  )
}

// RepoPicker lists the repositories of one source, to pick one for a new
// service: the GitHub App, or one of the git connections. It loads a
// source's list once: each load asks the host.
export function RepoPicker({ selected, onPick }: { selected: string; onPick: (r: GitHubRepository) => void }) {
  const [info, setInfo] = useState<GitHubInfo | null>(null)
  const [conns, setConns] = useState<GitConnection[] | null>(null)
  const [source, setSource] = useState('')
  const [repos, setRepos] = useState<GitHubRepository[] | null>(null)
  const [error, setError] = useState('')
  const [query, setQuery] = useState('')
  const search = useRef<HTMLInputElement>(null)
  const appReady = !!info?.connected && info.installations.length > 0
  const ready = appReady || (conns?.length ?? 0) > 0

  // The dialog focused its first field before the picker loaded: start in
  // the search instead, unless something was typed there already.
  useEffect(() => {
    const at = document.activeElement
    if (ready && (!(at instanceof HTMLInputElement) || at.value === '')) search.current?.focus()
  }, [ready])

  useEffect(() => {
    let stale = false
    Promise.all([api.github(), api.gitConnections().catch(() => [] as GitConnection[])])
      .then(([i, c]) => {
        if (stale) return
        setInfo(i)
        setConns(c)
        setSource(i.connected && i.installations.length > 0 ? 'github' : (c[0]?.id ?? ''))
      })
      .catch((e: unknown) => !stale && setError(e instanceof Error ? e.message : String(e)))
    return () => {
      stale = true
    }
  }, [])

  useEffect(() => {
    if (!source) return
    let stale = false
    setRepos(null)
    setError('')
    const load = source === 'github' ? api.githubRepositories() : api.gitConnectionRepositories(source)
    load
      .then((r) => !stale && setRepos(r))
      .catch((e: unknown) => !stale && setError(e instanceof Error ? e.message : String(e)))
    return () => {
      stale = true
    }
  }, [source])

  const shown = useMemo(() => {
    const q = query.trim().toLowerCase()
    return (repos ?? []).filter((r) => !q || r.full_name.toLowerCase().includes(q)).slice(0, 6)
  }, [repos, query])

  if (error && !ready) return <ErrorNote>{error}</ErrorNote>
  if (!info || !conns) return <div className="h-9 animate-pulse rounded-lg bg-raised/60" />
  if (!ready) {
    if (info.connected) {
      return (
        <div className="flex items-center justify-between gap-3 rounded-lg border border-dashed border-line-strong px-3 py-2.5 text-xs text-zinc-500">
          <span>The GitHub App is not installed on any account yet.</span>
          <a href={info.install_url} className="shrink-0 text-accent-strong hover:underline">Install it</a>
        </div>
      )
    }
    return (
      <div className="flex items-center justify-between gap-3 rounded-lg border border-dashed border-line-strong px-3 py-2.5 text-xs text-zinc-500">
        <span>Connect GitHub, GitLab, Gitea or Bitbucket to pick a repository here and build private ones.</span>
        <Link to="/settings#git" className="shrink-0 text-accent-strong hover:underline">Connect</Link>
      </div>
    )
  }
  return (
    <div className="overflow-hidden rounded-lg border border-line">
      <div className="flex items-center gap-2 border-b border-line bg-canvas/60 px-2.5">
        <Icon name="search" className="size-3.5 text-zinc-500" />
        <input ref={search} value={query} onChange={(e) => setQuery(e.target.value)} placeholder="Search your repositories" aria-label="Search repositories"
          spellCheck={false} className="h-9 min-w-0 flex-1 bg-transparent text-sm text-zinc-100 placeholder:text-zinc-600 focus:outline-none" />
        {(appReady ? 1 : 0) + conns.length > 1 && (
          <select value={source} onChange={(e) => { setSource(e.target.value); setQuery('') }} aria-label="Repository source"
            className="h-7 max-w-[45%] truncate rounded-md border border-line bg-canvas px-1.5 text-xs text-zinc-300 outline-none focus:border-accent">
            {appReady && <option value="github">GitHub</option>}
            {conns.map((c) => <option key={c.id} value={c.id}>{providerName[c.provider]}: {connAddress(c)}</option>)}
          </select>
        )}
      </div>
      {error ? (
        <div className="p-2"><ErrorNote>{error}</ErrorNote></div>
      ) : repos === null ? (
        <div className="space-y-1 p-2">{[0, 1, 2].map((i) => <div key={i} className="h-8 animate-pulse rounded-md bg-raised/60" />)}</div>
      ) : shown.length === 0 ? (
        <div className="px-3 py-3 text-xs text-zinc-500">{repos.length === 0 ? (source === 'github' ? 'The app reaches no repositories yet.' : 'This connection reaches no repositories yet.') : `No repository matches “${query}”.`}</div>
      ) : (
        <ul className="max-h-56 overflow-y-auto p-1">
          {shown.map((r) => {
            const on = selected === r.url
            return (
              <li key={r.full_name}>
                <button type="button" onClick={() => onPick(r)}
                  className={`flex w-full items-center justify-between gap-3 rounded-md px-2.5 py-1.5 text-left text-sm ${on ? 'bg-accent/15 text-zinc-100' : 'text-zinc-300 hover:bg-hover'}`}>
                  <span className="flex min-w-0 items-center gap-2">
                    <Icon name={r.private ? 'lock' : 'git'} className="size-3.5 shrink-0 text-zinc-500" />
                    <span className="truncate">{r.full_name}</span>
                  </span>
                  <span className="flex shrink-0 items-center gap-2 text-xs text-zinc-500">
                    {r.pushed_at && <Time iso={r.pushed_at} />}
                    {on && <Icon name="check" className="size-3.5 text-accent-strong" />}
                  </span>
                </button>
              </li>
            )
          })}
        </ul>
      )}
    </div>
  )
}

export const providerName: Record<GitConnection['provider'], string> = {
  gitlab: 'GitLab',
  gitea: 'Gitea / Forgejo',
  bitbucket: 'Bitbucket',
}

// connAddress is where a connection points: its URL, plus the workspace
// for Bitbucket.
export const connAddress = (c: GitConnection) =>
  c.base_url.replace(/^https?:\/\//, '').replace(/\/+$/, '') + (c.provider === 'bitbucket' && c.workspace ? `/${c.workspace}` : '')
