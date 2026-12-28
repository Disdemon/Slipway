import { useMemo, useState, type ReactNode } from 'react'
import { api, can, type AIRequest, type User } from '../api'
import { useName } from '../brand'
import { useResource } from '../live'
import { Link } from '../router'
import { Button, ErrorNote, Icon, Loading } from '../ui'
import { Frame } from './SignIn'

const select = 'h-9 w-full rounded-lg border border-line bg-canvas px-2.5 text-sm text-zinc-200 outline-none focus:border-accent'

// ConnectPage is where an AI tool sends its person to sign in (ADR-106): it
// says who asks, and lets the person choose how far the tool reaches.
export function ConnectPage({ user, onSignOut }: { user: User; onSignOut: () => void }): ReactNode {
  const name = useName()
  const request = useMemo<AIRequest>(() => {
    const q = new URLSearchParams(window.location.search)
    const of = (k: string) => q.get(k) ?? ''
    return { client_id: of('client_id'), redirect_uri: of('redirect_uri'), response_type: of('response_type'), code_challenge: of('code_challenge'),
      code_challenge_method: of('code_challenge_method'), resource: of('resource'), state: of('state') }
  }, [])
  const asked = useResource(['connect', request], () => api.checkConnect(request), { once: true })
  const projects = useResource(['projects'], api.projects)
  const mayChange = can(user, 'developer')
  const [readOnly, setReadOnly] = useState(false)
  const [project, setProject] = useState('')
  const [busy, setBusy] = useState<'yes' | 'no' | ''>('')
  const [error, setError] = useState('')
  const [done, setDone] = useState('')

  if (asked.error) {
    return (
      <Frame title="This tool can't sign in" subtitle={`Nothing was given access to ${name}.`}>
        <ErrorNote>{asked.error}</ErrorNote>
        <p className="text-sm text-zinc-400">Go back to the tool and connect again. If it keeps failing, use an <Link to="/settings#tokens" className="text-zinc-200 underline">API token</Link>.</p>
      </Frame>
    )
  }
  if (!asked.data) return <Frame title="Checking who asks" subtitle="One moment."><Loading rows={3} className="" /></Frame>

  const { tool, returns_to: site } = asked.data
  if (done) {
    return (
      <Frame title={done === 'yes' ? `${tool.name} is connected` : `${tool.name} was not let in`} subtitle="You can close this page and go back to it.">
        <p className="text-sm text-zinc-400">See or disconnect your tools any time in <Link to="/settings#tools" className="text-zinc-200 underline">Settings, AI tools</Link>.</p>
      </Frame>
    )
  }
  const answer = async (allow: boolean) => {
    setBusy(allow ? 'yes' : 'no')
    setError('')
    try {
      const { redirect } = await api.answerConnect({ request, allow, read_only: readOnly || !mayChange, projects: project ? [project] : undefined })
      setDone(allow ? 'yes' : 'no')
      window.location.assign(redirect)
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
      setBusy('')
    }
  }
  return (
    <Frame title={`Let ${tool.name} use ${name}?`} subtitle={<>As <span className="text-zinc-200">{user.email}</span>. <button type="button" onClick={onSignOut} className="underline hover:text-zinc-200">Not you?</button></>}>
      <div className="space-y-4">
        <label className="block space-y-1.5">
          <span className="text-sm text-zinc-300">What it may do</span>
          <select value={readOnly || !mayChange ? 'read' : 'write'} onChange={(e) => setReadOnly(e.target.value === 'read')} disabled={!mayChange} className={select}>
            {mayChange && <option value="write">Look, and make changes</option>}
            <option value="read">Only look</option>
          </select>
          <span className="block text-xs text-zinc-500">
            {readOnly || !mayChange ? 'It reads apps, logs and numbers, and can change nothing.' : 'It can add apps from templates and start backups. Changes to apps you have wait for approval in production and happen at once elsewhere, unless your team set other rules.'}
          </span>
        </label>
        <label className="block space-y-1.5">
          <span className="text-sm text-zinc-300">Where</span>
          <select value={project} onChange={(e) => setProject(e.target.value)} className={select}>
            <option value="">Every project you can open</option>
            {projects.data?.map((p) => <option key={p.id} value={p.name}>Only {p.name}</option>)}
          </select>
        </label>
      </div>
      <div className="flex gap-2.5 rounded-lg border border-amber-500/25 bg-amber-500/10 px-3 py-2.5 text-sm text-amber-200">
        <Icon name="lock" className="mt-0.5 size-4 shrink-0" />
        <p>
          Allow this only if you just connected {tool.name} yourself. {tool.site ? <><b className="font-medium">{tool.site}</b> vouches for its name.</> : 'It chose that name itself, and nobody checked it.'}{' '}
          After you answer, your browser goes to {site ? <b className="font-medium">{site}</b> : 'an app on this computer'}.
        </p>
      </div>
      {error && <ErrorNote>{error}</ErrorNote>}
      <div className="grid grid-cols-2 gap-2">
        <Button className="h-10" busy={busy === 'no'} disabled={!!busy} onClick={() => answer(false)}>Don't allow</Button>
        <Button className="h-10" variant="primary" busy={busy === 'yes'} disabled={!!busy} onClick={() => answer(true)}>Allow</Button>
      </div>
    </Frame>
  )
}
