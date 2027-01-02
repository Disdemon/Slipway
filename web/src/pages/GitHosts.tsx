import { useState, type FormEvent } from 'react'
import { api, type GitConnection, type GitProvider } from '../api'
import { useResource } from '../live'
import { Button, Card, Confirm, ErrorNote, Icon, Input, Time } from '../ui'
import { connAddress, providerName } from './GitHub'

// Git hosts: an access token for GitLab, Gitea/Forgejo or a Bitbucket
// workspace, beside the GitHub App. DokForge uses it for the repository
// picker, adds its webhook, and posts statuses and preview comments.

const tokenHint: Record<GitProvider, string> = {
  gitlab: 'A personal, group or project access token with the api scope. Maintainer role is needed to add webhooks.',
  gitea: 'An access token with write:repository and write:issue, of a user who administers the repositories.',
  bitbucket: 'A workspace access token with repository, pull request and webhook scopes (admin scopes to check fork authors).',
}

export function GitHostsCard({ admin }: { admin: boolean }) {
  const conns = useResource(['git-connections'], api.gitConnections)
  const [remove, setRemove] = useState<GitConnection | null>(null)
  const list = conns.data ?? []
  const noHooks = list.length > 0 && list.every((c) => !c.hook_url)

  return (
    <Card title={<span className="flex items-center gap-2"><Icon name="git" className="size-4 text-zinc-400" />Git hosts</span>}>
      <div className="space-y-4 px-5 py-4">
        <p className="text-sm leading-relaxed text-zinc-400">
          Connect GitLab, Gitea / Forgejo or Bitbucket with an access token to pick repositories when you create a service.
          DokForge adds its webhook to the repositories, posts build and deploy statuses on commits, and comments on previews.
        </p>
        {conns.error && <ErrorNote>{conns.error}</ErrorNote>}
        {noHooks && (
          <div className="rounded-lg border border-amber-500/25 bg-amber-500/10 px-3 py-2.5 text-sm text-amber-200">
            DokForge has no public URL, so it cannot add webhooks: add them to repositories by hand.
          </div>
        )}
        {list.length > 0 && (
          <ul className="divide-y divide-line rounded-lg border border-line">
            {list.map((c) => (
              <li key={c.id} className="flex items-center justify-between gap-3 px-3 py-2.5 text-sm">
                <div className="min-w-0">
                  <div className="truncate text-zinc-100">{providerName[c.provider]} <span className="font-mono text-xs text-zinc-400">{connAddress(c)}</span></div>
                  <div className="text-xs text-zinc-500">{c.account} · connected <Time iso={c.created_at} /></div>
                </div>
                {admin && <Button variant="ghost" size="sm" onClick={() => setRemove(c)}>Remove</Button>}
              </li>
            ))}
          </ul>
        )}
        {conns.data && list.length === 0 && !admin && <p className="text-sm text-zinc-500">No git hosts connected.</p>}
        {admin && <ConnectForm onAdded={conns.reload} />}
      </div>
      {remove && (
        <Confirm
          title={`Remove ${providerName[remove.provider]} ${connAddress(remove)}?`}
          body="DokForge forgets the token: the repository picker stops listing its repositories, and statuses and preview comments stop. Webhooks it added stay on the repositories; delete them there."
          confirm="Remove"
          danger
          onConfirm={async () => {
            await api.removeGitConnection(remove.id)
            conns.reload()
          }}
          onClose={() => setRemove(null)}
        />
      )}
    </Card>
  )
}

function ConnectForm({ onAdded }: { onAdded: () => void }) {
  const [provider, setProvider] = useState<GitProvider>('gitlab')
  const [url, setUrl] = useState('')
  const [workspace, setWorkspace] = useState('')
  const [token, setToken] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError('')
    try {
      await api.addGitConnection({
        provider,
        url: provider === 'bitbucket' ? undefined : url.trim() || undefined,
        workspace: provider === 'bitbucket' ? workspace.trim() : undefined,
        token: token.trim(),
      })
      setUrl('')
      setWorkspace('')
      setToken('')
      onAdded()
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }

  return (
    <form onSubmit={submit} className="space-y-3 rounded-lg border border-line bg-canvas/60 p-3">
      <div className="flex flex-wrap gap-2">
        <select value={provider} onChange={(e) => setProvider(e.target.value as GitProvider)} aria-label="Git host"
          className="h-8 rounded-lg border border-line bg-canvas px-2 text-sm text-zinc-200 outline-none focus:border-accent">
          <option value="gitlab">{providerName.gitlab}</option>
          <option value="gitea">{providerName.gitea}</option>
          <option value="bitbucket">{providerName.bitbucket}</option>
        </select>
        {provider !== 'bitbucket' && (
          <Input mono value={url} onChange={(e) => setUrl(e.target.value)} required={provider === 'gitea'} aria-label="URL"
            placeholder={provider === 'gitlab' ? 'https://gitlab.com' : 'https://codeberg.org'} className="min-w-0 flex-1" />
        )}
        {provider === 'bitbucket' && (
          <Input mono value={workspace} onChange={(e) => setWorkspace(e.target.value)} required aria-label="Workspace"
            placeholder="Workspace, such as acme" className="min-w-0 flex-1" />
        )}
      </div>
      <div className="flex flex-wrap gap-2">
        <Input type="password" value={token} onChange={(e) => setToken(e.target.value)} required autoComplete="off" aria-label="Access token"
          placeholder="Access token" className="min-w-0 flex-1" />
        <Button type="submit" variant="primary" busy={busy} disabled={!token.trim()}>Connect</Button>
      </div>
      <p className="text-xs text-zinc-500">{tokenHint[provider]}</p>
      {error && <ErrorNote>{error}</ErrorNote>}
    </form>
  )
}
