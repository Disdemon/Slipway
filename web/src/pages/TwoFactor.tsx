import { useEffect, useState, type FormEvent } from 'react'
import { api, type TOTPSetup, type User } from '../api'
import { useResource } from '../live'
import { navigate } from '../router'
import { Button, Card, CopyButton, ErrorNote, Field, Icon, Input, Modal } from '../ui'

// Two-factor sign-in with an authenticator app, and its recovery codes.
// See ADR-022.

const nudgeKey = 'slipway.twoFactorNudgeHiddenUntil'

// TwoFactorBanner asks the member to turn two-factor sign-in on, until they
// do or hide it for a fortnight.
export function TwoFactorBanner({ user }: { user: User }) {
  const [hidden, setHidden] = useState(() => Number(localStorage.getItem(nudgeKey) ?? 0) > Date.now())
  if (user.totp || (user.passkeys ?? 0) > 0 || (user.sso?.length ?? 0) > 0 || hidden) return null
  return (
    <div className="flex shrink-0 flex-wrap items-center gap-x-4 gap-y-2 border-b border-amber-900/50 bg-amber-950/20 px-4 py-2 text-sm">
      <Icon name="lock" className="size-4 shrink-0 text-amber-300" />
      <span className="min-w-0 flex-1 text-amber-100">
        Protect your account: turn on two-factor sign-in, so a password alone is not enough to get in.
      </span>
      <Button size="sm" variant="primary" onClick={() => navigate('/settings#two-factor')}>Set up</Button>
      <Button size="sm" variant="ghost" onClick={() => {
        localStorage.setItem(nudgeKey, String(Date.now() + 14 * 24 * 3600 * 1000))
        setHidden(true)
      }}>Not now</Button>
    </div>
  )
}

export function TwoFactorCard({ user, onChange }: { user: User; onChange: (totp: boolean) => void }) {
  const status = useResource(() => api.totpStatus(), [user.totp])
  const [setup, setSetup] = useState(false)
  const [confirm, setConfirm] = useState<'disable' | 'codes' | null>(null)
  const [codes, setCodes] = useState<string[] | null>(null)
  const on = status.data?.enabled ?? user.totp ?? false
  // The banner's Set up opens Settings at this card.
  useEffect(() => {
    if (location.hash === '#two-factor') document.getElementById('two-factor')?.scrollIntoView({ block: 'center' })
  }, [])
  return (
    <Card title={<span id="two-factor">Two-factor sign-in</span>}>
      <div className="space-y-3 px-5 py-4 text-sm">
        {status.error && <ErrorNote>{status.error}</ErrorNote>}
        {on ? (
          <>
            <p className="flex items-center gap-2 text-zinc-300">
              <span className="size-2 rounded-full bg-emerald-400" aria-hidden /> On. Signing in asks for a code from your authenticator app.
            </p>
            <p className="text-zinc-400">
              {status.data?.recovery_codes ?? '…'} recovery codes left, for when your phone is not at hand.
              {status.data && status.data.recovery_codes <= 3 && <span className="text-amber-300"> Make new ones before they run out.</span>}
            </p>
            <div className="flex flex-wrap gap-2">
              <Button onClick={() => setConfirm('codes')}>New recovery codes</Button>
              <Button variant="ghost" onClick={() => setConfirm('disable')}>Turn off</Button>
            </div>
          </>
        ) : (
          <>
            <p className="text-zinc-400">
              Off. Turn it on to need a code from an authenticator app, such as 1Password, Google Authenticator or Authy, as
              well as your password: in the dashboard and in <code className="text-zinc-300">slip login</code>. API tokens keep working.
            </p>
            <Button variant="primary" onClick={() => setSetup(true)}><Icon name="lock" /> Set up</Button>
          </>
        )}
      </div>
      {setup && (
        <SetupDialog onClose={() => setSetup(false)} onEnabled={() => { onChange(true); status.reload() }} />
      )}
      {confirm && (
        <ConfirmDialog
          kind={confirm}
          onClose={() => setConfirm(null)}
          onDone={(fresh) => {
            setConfirm(null)
            if (fresh) setCodes(fresh)
            else onChange(false)
            status.reload()
          }}
        />
      )}
      {codes && (
        <Modal title="New recovery codes" onClose={() => setCodes(null)}>
          <RecoveryCodes codes={codes} onDone={() => setCodes(null)} />
        </Modal>
      )}
    </Card>
  )
}

// SetupDialog turns two-factor sign-in on. onEnabled runs as soon as it is
// on; the recovery codes show until onClose.
export function SetupDialog({ onClose, onEnabled }: { onClose: () => void; onEnabled: () => void }) {
  const secret = useResource<TOTPSetup>(() => api.totpSetup(), [])
  const [code, setCode] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [codes, setCodes] = useState<string[] | null>(null)

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    if (!secret.data) return
    setBusy(true)
    setError('')
    try {
      setCodes(await api.totpEnable(secret.data.secret, code))
      onEnabled()
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    }
    setBusy(false)
  }

  if (codes) {
    return (
      <Modal title="Two-factor sign-in is on" onClose={onClose}>
        <RecoveryCodes codes={codes} onDone={onClose} />
      </Modal>
    )
  }
  return (
    <Modal title="Set up two-factor sign-in" onClose={onClose}>
      <form onSubmit={submit} className="space-y-4 text-sm">
        <p className="text-zinc-400">Scan this with your authenticator app, then enter the code it shows.</p>
        {secret.error && <ErrorNote>{secret.error}</ErrorNote>}
        {secret.data ? (
          <div className="flex flex-col items-center gap-3 sm:flex-row sm:items-start">
            <img alt="QR code to scan with an authenticator app" className="size-44 shrink-0 rounded-lg bg-white p-1"
              src={`data:image/svg+xml;utf8,${encodeURIComponent(secret.data.qr)}`} />
            <div className="min-w-0 space-y-1.5 text-xs text-zinc-500">
              <div>Can't scan it? Type this key into the app:</div>
              <div className="flex items-center gap-1">
                <code className="min-w-0 break-all rounded bg-canvas px-2 py-1 font-mono text-zinc-200">{secret.data.secret.match(/.{1,4}/g)?.join(' ')}</code>
                <CopyButton text={secret.data.secret} />
              </div>
              <div>It is time-based, with 6 digits, every 30 seconds.</div>
            </div>
          </div>
        ) : (
          !secret.error && <div className="grid h-44 place-items-center text-zinc-500">Making a key…</div>
        )}
        <Field label="Code from the app">
          <Input autoFocus required inputMode="numeric" autoComplete="one-time-code" maxLength={8} placeholder="123456" mono
            value={code} onChange={(e) => setCode(e.target.value)} />
        </Field>
        {error && <ErrorNote>{error}</ErrorNote>}
        <div className="flex justify-end gap-2">
          <Button variant="ghost" onClick={onClose}>Cancel</Button>
          <Button type="submit" variant="accent" busy={busy} disabled={!secret.data}>Turn on</Button>
        </div>
      </form>
    </Modal>
  )
}

// ConfirmDialog asks for the password and a code again, to turn two-factor
// sign-in off or make new recovery codes.
function ConfirmDialog({ kind, onClose, onDone }: {
  kind: 'disable' | 'codes'
  onClose: () => void
  onDone: (codes?: string[]) => void
}) {
  const [password, setPassword] = useState('')
  const [code, setCode] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError('')
    try {
      if (kind === 'disable') {
        await api.totpDisable(password, code)
        onDone()
      } else {
        onDone(await api.totpRecoveryCodes(password, code))
      }
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
      setBusy(false)
    }
  }
  return (
    <Modal title={kind === 'disable' ? 'Turn off two-factor sign-in?' : 'Make new recovery codes?'} onClose={onClose}>
      <form onSubmit={submit} className="space-y-4 text-sm">
        <p className="text-zinc-400">
          {kind === 'disable'
            ? 'Signing in will need only your password again. Your recovery codes stop working.'
            : 'Your old recovery codes stop working at once.'}{' '}
          Confirm it is you:
        </p>
        <Field label="Password">
          <Input type="password" autoFocus required autoComplete="current-password" value={password} onChange={(e) => setPassword(e.target.value)} />
        </Field>
        <Field label="Code from your authenticator app, or a recovery code">
          <Input required autoComplete="one-time-code" maxLength={64} mono value={code} onChange={(e) => setCode(e.target.value)} />
        </Field>
        {error && <ErrorNote>{error}</ErrorNote>}
        <div className="flex justify-end gap-2">
          <Button variant="ghost" onClick={onClose}>Cancel</Button>
          <Button type="submit" variant={kind === 'disable' ? 'danger' : 'accent'} busy={busy}>
            {kind === 'disable' ? 'Turn off' : 'Make new codes'}
          </Button>
        </div>
      </form>
    </Modal>
  )
}

function RecoveryCodes({ codes, onDone }: { codes: string[]; onDone: () => void }) {
  const text = codes.join('\n') + '\n'
  return (
    <div className="space-y-4 text-sm">
      <p className="text-zinc-400">
        Save these recovery codes somewhere safe, such as a password manager. Each signs you in once without your phone.
        They are <span className="text-zinc-200">shown this once</span>. Without your phone and these codes, there is no
        way back into this account.
      </p>
      <ul className="grid grid-cols-2 gap-x-6 gap-y-1 rounded-xl border border-line bg-canvas p-4 font-mono text-zinc-100">
        {codes.map((c) => <li key={c}>{c}</li>)}
      </ul>
      <div className="flex flex-wrap justify-between gap-2">
        <div className="flex gap-2">
          <CopyButton text={text} label="Copy all" />
          <Button variant="ghost" size="sm" onClick={() => {
            const a = document.createElement('a')
            a.href = URL.createObjectURL(new Blob([text], { type: 'text/plain' }))
            a.download = `slipway-recovery-codes-${location.hostname}.txt`
            a.click()
            URL.revokeObjectURL(a.href)
          }}>Download</Button>
        </div>
        <Button variant="primary" onClick={onDone}>I saved them</Button>
      </div>
    </div>
  )
}
