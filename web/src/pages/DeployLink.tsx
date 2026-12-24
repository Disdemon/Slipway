import { useState } from 'react'
import { api } from '../api'
import type { Service } from '../api'
import { useResource } from '../live'
import { Button, Code, Confirm, CopyButton, ErrorNote, Time, toast } from '../ui'

// DeployLink is the address that deploys a service when something posts to
// it, for Developers and up: whoever has it can deploy. See
// docs/adr/0067-deploy-links.md.
export function DeployLink({ s }: { s: Service }) {
  const env = s.environment ?? ''
  const res = useResource(['deploy-link', s.project, env, s.name], () => api.deployLink(s.project, env, s.name), { once: true })
  const [show, setShow] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [ask, setAsk] = useState<'replace' | 'delete' | null>(null)

  const link = res.data
  const url = link?.path ? link.url ?? location.origin + link.path : ''
  const pinned = s.spec.image.includes('@')
  const what = s.git
    ? s.git.repository === 'upload' ? <>builds the code uploaded last and deploys it</> : <>builds the newest commit of <Code>{s.git.branch || 'main'}</Code> and deploys it</>
    : pinned ? <>deploys <Code>{s.spec.image}</Code> again</> : <>gets the newest <Code>{s.spec.image}</Code> and deploys it</>
  const create = async () => {
    await api.newDeployLink(s.project, env, s.name)
    setShow(false)
    res.reload()
  }

  if (res.error) return <ErrorNote>{res.error}</ErrorNote>
  if (!link) return <div className="h-24 animate-pulse rounded-xl border border-line bg-raised/40" />
  if (!url) {
    return (
      <div className="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-line px-4 py-3">
        <p className="min-w-0 flex-1 basis-60 text-sm text-zinc-400">
          Let another tool deploy this app, such as the one that builds it. Calling the link {what}.
        </p>
        <Button busy={busy} onClick={async () => {
          setBusy(true)
          setError('')
          await create().catch((e) => setError(e instanceof Error ? e.message : String(e)))
          setBusy(false)
        }}>Create a link</Button>
        {error && <div className="basis-full"><ErrorNote>{error}</ErrorNote></div>}
      </div>
    )
  }
  const hidden = url.replace(/\/deploy\/.*/, '/deploy/••••••••')
  const row = (label: string, text: string, copy: string, what: string) => (
    <div className="flex flex-wrap items-center gap-x-3 px-4 py-2">
      <span className="w-20 shrink-0 text-xs text-zinc-500 max-sm:w-full">{label}</span>
      <code className={`min-w-0 flex-1 font-mono text-xs text-zinc-200 ${show ? 'break-all' : 'truncate'}`}>{text}</code>
      {label === 'Link' && <Button size="sm" variant="ghost" onClick={() => setShow((v) => !v)}>{show ? 'Hide' : 'Show'}</Button>}
      <CopyButton text={copy} label={what} />
    </div>
  )
  return (
    <div className="space-y-2">
      <div className="divide-y divide-line overflow-hidden rounded-xl border border-line">
        {row('Link', show ? url : hidden, url, 'Copy')}
        {row('Command', `curl -X POST "${show ? url : hidden}"`, `curl -X POST "${url}"`, 'Copy')}
        <div className="flex flex-wrap items-center gap-x-1 gap-y-2 px-4 py-2">
          <span className="mr-auto text-xs text-zinc-500">{link.used_at ? <>Last used: <Time iso={link.used_at} /></> : 'Not used yet'}</span>
          <Button size="sm" variant="ghost" onClick={() => setAsk('replace')}>Replace</Button>
          <Button size="sm" variant="ghost" onClick={() => setAsk('delete')}>Delete</Button>
        </div>
      </div>
      <p className="text-xs text-zinc-300">Keep it secret: anyone who has the full link can deploy this app.</p>
      <p className="text-xs text-zinc-500">
        Each call {what}. Opening it in a browser does nothing.
        {!s.git && !pinned && <> To switch to another tag, add it to the end, such as <Code>?tag=1.4.2</Code>. The app then stays on that tag.</>}
      </p>
      {ask && (
        <Confirm title={ask === 'replace' ? 'Replace the deploy link?' : 'Delete the deploy link?'} danger={ask === 'delete'}
          body={ask === 'replace' ? 'The link you have now stops working at once. Tools that use it need the new one.' : 'It stops working at once. Tools that use it can no longer deploy this app.'}
          confirm={ask === 'replace' ? 'Replace' : 'Delete'}
          onConfirm={async () => {
            if (ask === 'delete') {
              await api.deleteDeployLink(s.project, env, s.name)
              res.reload()
            } else await create()
            toast(ask === 'delete' ? 'Deploy link deleted' : 'New deploy link made')
          }} onClose={() => setAsk(null)} />
      )}
    </div>
  )
}
