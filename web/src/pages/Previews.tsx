import { useEffect, useState, type FormEvent } from 'react'
import { api, PRODUCTION, type Project, type Service } from '../api'
import { changed } from '../changed'
import { useCluster } from '../cluster'
import { readEnv, writeEnv } from '../dotenv'
import { minutesText } from '../diagnose'
import { sleepChoices } from './Sleep'
import { useCan } from '../me'
import { Button, Card, Code, Confirm, ErrorNote, Field, Icon, Input, Modal, Pill, toast } from '../ui'
import { Editor } from '../Editor'
import { Link, navigate, projectPath } from '../router'
import { cleanHost } from './AddDomain'
import { NewPreview } from './NewPreview'

// Previews, on and off and how. See
// docs/adr/0009-preview-environments.md.

// Names of variables that look like credentials, which previews would copy.
const sensitive = /PASSWORD|SECRET|TOKEN|API_?KEY|PRIVATE|DATABASE_URL|DSN|CREDENTIALS/i

const days = (hours: number) => (hours % 24 ? `${hours} hours` : hours === 24 ? '1 day' : `${hours / 24} days`)

const select = 'h-9 w-full rounded-lg border border-line-strong bg-canvas px-2.5 text-sm text-zinc-100 focus:border-accent focus:outline-none'

export function PreviewsCard({ project: p, services }: { project: Project; services: Service[] }) {
  const deploy = useCan('developer')
  const { reload } = useCluster()
  const [editing, setEditing] = useState(false)
  const [off, setOff] = useState(false)
  const [making, setMaking] = useState(false)
  const settings = p.previews
  const base = settings?.base || PRODUCTION
  const git = services.some((s) => s.git)
  const running = (p.environments ?? []).filter((e) => e.preview).length
  const leaks = services.filter((s) => s.environment === base).flatMap((s) =>
    Object.entries(s.spec.env ?? {}).filter(([k, v]) => sensitive.test(k) && !v.includes('${{')).map(([k]) => `${s.name}.${k}`))
  return (
    <Card title="Previews" actions={settings
      ? <>{deploy && <Button size="sm" onClick={() => setMaking(true)}><Icon name="plus" className="size-3.5" /> New preview</Button>}{deploy && <Button size="sm" variant="ghost" onClick={() => setEditing(true)}>Change</Button>}{deploy && <Button size="sm" variant="ghost" onClick={() => setOff(true)}>Turn off</Button>}<Pill tone="ok">on</Pill></>
      : deploy && services.length > 0 && <Button size="sm" onClick={() => setEditing(true)}>Turn on</Button>}>
      <div className="space-y-4 px-5 py-4 text-sm">
        {settings ? (
          <>
            <dl className="grid grid-cols-2 gap-x-6 gap-y-3 sm:grid-cols-4">
              <div><dt className="text-xs text-zinc-500">Copies</dt><dd>{base}</dd></div>
              <div><dt className="text-xs text-zinc-500">Domain</dt><dd className="truncate font-mono text-xs leading-5" title={`*.${settings.domain}`}>*.{settings.domain}</dd></div>
              <div><dt className="text-xs text-zinc-500">At most</dt><dd>{settings.max} at once</dd></div>
              <div><dt className="text-xs text-zinc-500">Removed after</dt><dd>{days(Math.round(settings.ttl_seconds / 3600))} without an update</dd></div>
              {!!settings.sleep_after_minutes && <div><dt className="text-xs text-zinc-500">Sleeps after</dt><dd>{minutesText(settings.sleep_after_minutes)} idle</dd></div>}
            </dl>
            <p className="text-zinc-400">
              Each pull request gets an environment <Code>pr-N</Code>: a copy of {base} without its secrets,
              at <span className="font-mono text-xs text-zinc-300">service-{p.name}-pr-N.{settings.domain}</span>.
              Make one of any other branch or image yourself.
            </p>
            {leaks.length > 0 && (
              <div role="note" className="rounded-lg border border-amber-500/25 bg-amber-500/10 px-4 py-3 text-amber-200">
                Previews copy {base}'s plain variables, including <span className="font-mono text-xs">{leaks.slice(0, 3).join(', ')}</span>
                {leaks.length > 3 && ` and ${leaks.length - 3} more`}. Make credentials secrets (lock icon in a service's Variables) so previews never get them.
              </div>
            )}
          </>
        ) : <p className="text-zinc-400">Give each pull request its own copy of {p.name}, built from its branch, with a link on the pull request. It goes away when the pull request closes. Any other branch, or an image, can have one too.{!git && ' Pull requests need an app from git.'}</p>}
      </div>
      {editing && <PreviewForm project={p} onClose={() => setEditing(false)} onSaved={() => { toast(settings ? 'Previews changed' : 'Previews are on'); reload() }} />}
      {making && <NewPreview project={p} services={services} onClose={() => setMaking(false)} onTurnedOn={reload} onMade={(env) => { setMaking(false); navigate(projectPath(p.name, env)) }} />}
      {off && (
        <Confirm title={`Turn off previews of ${p.name}?`} danger confirm="Turn off"
          body={running ? <>The {running === 1 ? 'preview that is' : `${running} previews that are`} up now {running === 1 ? 'is' : 'are'} removed, with {running === 1 ? 'its' : 'their'} data. Your other environments are not touched.</> : <>Pull requests, branches and images get no preview any more. Your other environments are not touched.</>}
          onConfirm={async () => {
            await api.disablePreviews(p.name)
            toast('Previews are off')
            reload()
          }}
          onClose={() => setOff(false)} />
      )}
    </Card>
  )
}

// next is for one who asked for a preview, which comes after this, and
// values the secrets previews go without, for one who came to give test
// values for them, and nothing else.
export function PreviewForm({ project: p, onClose, onSaved, next, values }: { project: Project; onClose: () => void; onSaved: () => void; next?: boolean; values?: string[] }) {
  const was = p.previews
  const [domain, setDomain] = useState(was?.domain ?? '')
  const [base, setBase] = useState(was?.base || PRODUCTION)
  const [max, setMax] = useState(String(was?.max ?? 5))
  const [hours, setHours] = useState(Math.round((was?.ttl_seconds ?? 72 * 3600) / 3600))
  const [sleep, setSleep] = useState(was?.sleep_after_minutes ?? 0)
  const [vars, setVars] = useState(writeEnv([...Object.entries(was?.env ?? {}), ...(values ?? []).filter((k) => !(k in (was?.env ?? {}))).map((k) => [k, ''])].map(([key, value]) => ({ key, value }))))
  const [more, setMore] = useState(!!vars || !!values)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const nodes = useCluster().data?.nodes ?? []
  const [address, setAddress] = useState('')
  const [free, setFree] = useState('')
  // With one server, its address is the one to point at.
  const only = nodes.length === 1
  useEffect(() => {
    if (only) api.freeDomain(p.name, PRODUCTION, 'preview').then((d) => { setAddress(d.address ?? ''); setFree(d.host.split('.').slice(1).join('.')) }).catch(() => {})
  }, [only, p.name])
  const host = cleanHost(domain).replace(/^\*\./, '')
  const lasting = (p.environments ?? []).filter((e) => !e.preview)
  const lives = [...new Set([24, 72, 168, 336, 720, hours])].sort((a, b) => a - b)
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setError('')
    const env: Record<string, string> = {}
    for (const { key, value, line } of readEnv(vars)) {
      if (!key || !line.includes('=')) return setError(`“${line}” is not NAME=value.`)
      // Those left empty stay as they were: not set.
      if (value || !values) env[key] = value
    }
    setBusy(true)
    try {
      const now = { base, domain: host, max: Number(max), ttl_seconds: hours * 3600, env, sleep_after_minutes: sleep }
      if (was) {
        await api.changePreviews(p.name, changed({
          ...now, base: was.base || PRODUCTION, domain: was.domain, max: was.max, env: was.env ?? {}, sleep_after_minutes: was.sleep_after_minutes ?? 0,
          ttl_seconds: Math.round(was.ttl_seconds / 3600) * 3600,
        }, now))
      } else await api.setPreviews(p.name, now)
      onSaved()
      if (!next) onClose()
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
      setBusy(false)
    }
  }
  return (
    <Modal title={values ? 'Test values for previews' : was ? 'Change previews' : next ? 'First, turn on previews' : 'Turn on previews'} onClose={onClose}>
      <form onSubmit={submit} className="space-y-4">
        {!was && <p className="text-sm text-zinc-400">A preview is a temporary copy of {p.name} at an address of its own, to try a branch, an image or a pull request without touching what is live.</p>}
        {values && <p className="text-sm text-zinc-400">Fill in what the apps need to start, and leave the rest empty. Every preview of {p.name} gets them.</p>}
        {!values && <><Field label="Domain for previews" hint={free && host === free ? 'A free address that already leads to your server: nothing to set up.' : <>Where you manage the domain, add an A record for <span className="font-mono text-zinc-300">*.{host || 'preview.example.com'}</span> with {address ? <>your server's address, <span className="font-mono text-zinc-300">{address}</span></> : 'the address of your server'}.</>}>
          <Input mono value={domain} onChange={(e) => setDomain(e.target.value)} placeholder="preview.example.com" required />
        </Field>
        {free && !host && <Button type="button" size="sm" onClick={() => setDomain(free)}><Icon name="globe" className="size-3.5" /> No domain? Use a free address</Button>}
        <Field label="Copy from">
          <select value={base} onChange={(e) => setBase(e.target.value)} className={select}>
            {lasting.map((e) => <option key={e.name}>{e.name}</option>)}
          </select>
        </Field>
        <div className="grid gap-3 sm:grid-cols-2">
          <Field label="Most at the same time"><Input inputMode="numeric" value={max} onChange={(e) => setMax(e.target.value.replace(/\D/g, ''))} required /></Field>
          <Field label="Remove without an update for">
            <select value={hours} onChange={(e) => setHours(Number(e.target.value))} className={select}>
              {lives.map((h) => <option key={h} value={h}>{days(h)}</option>)}
            </select>
          </Field>
        </div>
        <Field label="Put to sleep when nobody visits" hint="Sleeping apps in a preview use no memory or CPU; its databases stay awake. The next visitor wakes them and waits while they start.">
          <select value={sleep} onChange={(e) => setSleep(Number(e.target.value))} className={select}>
            <option value={0}>Same as the app it copies</option>
            {sleepChoices(sleep).map((n) => <option key={n} value={n}>After {minutesText(n)}</option>)}
          </select>
        </Field></>}
        {more ? (
          <Field label="Variables of every preview" hint="One NAME=value per line. They win over what is copied. For test values: they are not secret.">
            <Editor value={vars} onChange={setVars} language="ini" wrap placeholder="PAYMENTS=test" aria-label="Variables of every preview"
              className="h-28 w-full resize-y rounded-lg border border-line-strong bg-canvas text-xs leading-relaxed text-zinc-100 focus-within:border-accent" />
          </Field>
        ) : (
          <button type="button" onClick={() => setMore(true)} className="flex items-center gap-1.5 text-sm text-zinc-400 hover:text-zinc-100">
            <Icon name="plus" className="size-3.5" /> Give previews variables of their own
          </button>
        )}
        {!values && <p className="text-xs text-zinc-500">Previews start with empty databases and files, and never get secrets. To follow pull requests and pushes, <Link to="/settings#git" className="text-accent-strong underline underline-offset-2">connect your git host</Link>.</p>}
        {error && <ErrorNote>{error}</ErrorNote>}
        <div className="flex justify-end gap-2">
          <Button variant="ghost" onClick={onClose}>Cancel</Button>
          <Button variant="accent" type="submit" busy={busy} disabled={!host || !Number(max)}>{values ? 'Save and update the preview' : was ? 'Save' : next ? 'Turn on and continue' : 'Turn on'}</Button>
        </div>
      </form>
    </Modal>
  )
}
